package issuercheck

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/secrets"
)

// Cipher seals under the fleet keyring ([secrets.Cipher]).
type Cipher interface {
	Encrypt(plaintext, aad string) (string, error)
	Decrypt(token, aad string) (string, error)
}

// Creates is the one write a sign-in makes ([coord.IssuerChecks]).
type Creates interface {
	CreateIssuerCheck(ctx context.Context, c coord.IssuerCheck) (coord.IssuerCheck, bool, error)
}

// ErrNothingToAskWith is a sign-in whose issuer gave no refresh token: nobody can ask
// about it, so its sessions end once the grace is over.
var ErrNothingToAskWith = errors.New("issuercheck: the issuer gave no refresh token with the sign-in")

// File keeps what the issuer is asked about the sign-in id with: the refresh token it
// answered the sign-in with, for who it named, asked at `asked`.
func File(ctx context.Context, records Creates, cipher Cipher, id uuid.UUID, who oidc.Identity,
	asked fleettime.Proved) error {

	if who.Refresh == "" {
		return ErrNothingToAskWith
	}
	sealed, err := seal(cipher, id, held{subject: who.Subject, token: who.Refresh})
	if err != nil {
		return err
	}
	_, created, err := records.CreateIssuerCheck(ctx, coord.IssuerCheck{ID: id, Sealed: sealed, Answered: asked})
	switch {
	case err != nil:
		return fmt.Errorf("issuercheck: keep the sign-in's refresh token: %w", err)
	case !created:
		return fmt.Errorf("issuercheck: sign-in %s has its refresh token already", id)
	}
	return nil
}

// held is what one record seals.
type held struct {
	subject string
	token   oidc.RefreshToken
}

// seal writes h as its subject, a line break and its token. NOT JSON, which writes
// some of a token's characters as six bytes and so breaks the record's bound; neither
// half can hold a line break (printable ASCII both, internal/oidc).
func seal(cipher Cipher, id uuid.UUID, h held) (string, error) {
	sealed, err := cipher.Encrypt(h.subject+"\n"+string(h.token), secrets.AADForIssuerCheck(id.String()))
	if err != nil {
		return "", fmt.Errorf("issuercheck: seal the refresh token: %w", err)
	}
	return sealed, nil
}

// unseal is [seal]'s inverse.
func unseal(cipher Cipher, c coord.IssuerCheck) (held, error) {
	plain, err := cipher.Decrypt(c.Sealed, secrets.AADForIssuerCheck(c.ID.String()))
	if err != nil {
		return held{}, fmt.Errorf("issuercheck: open the refresh token of sign-in %s: %w", c.ID, err)
	}
	subject, token, ok := strings.Cut(plain, "\n")
	if !ok || subject == "" || token == "" {
		return held{}, fmt.Errorf("issuercheck: sign-in %s holds no subject and token", c.ID)
	}
	return held{subject: subject, token: oidc.RefreshToken(token)}, nil
}
