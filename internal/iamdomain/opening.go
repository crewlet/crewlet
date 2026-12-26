package iamdomain

import (
	"context"
	"slices"
)

// OPENING A SESSION FOR ANOTHER NODE, beside ending one (ending.go): a node whose
// own identity copy is out of service checks a password itself, on the row a data
// node answered, and that data node publishes what the sign-in writes
// (internal/estate). JUDGED HERE LIKE THIS NODE'S OWN, in the record's snapshot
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
	s.Person.Grants = nil
	s.Person.Credentials = slices.DeleteFunc(slices.Clone(s.Person.Credentials), func(c Credential) bool {
		return !c.RevokedAt.IsZero() || !slices.Contains(signInMethods, c.Method)
	})
	return s
}
