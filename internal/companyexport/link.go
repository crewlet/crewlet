package companyexport

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/secrets"
)

// LinkRoute is the dashboard's export screen, a fragment route of its shell.
// The link carries `<id>.<secret>` in the FRAGMENT, which no browser sends,
// so no proxy log holds the secret.
const LinkRoute = "/dashboard#/export/"

// sealed is what an export's record holds sealed: the person the link is
// mailed to, by id (never an address, which the directory holds and the mail
// reads when it goes), and the link's secret, so the link can be mailed or
// shown once the archive is ready.
type sealed struct {
	Recipient string `json:"recipient,omitempty"`
	Secret    string `json:"secret"`
}

// newSecret is a link's secret: 32 random bytes, URL-safe base64.
func newSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails: crypto/rand crashes the program instead
	return base64.RawURLEncoding.EncodeToString(b)
}

// verifier is what a presented secret is held to, bound to the export. Not
// to the company's name, which a rename changes: the records are the
// company's own (its coordination store), so a link never reaches another's.
func verifier(id uuid.UUID, secret string) string {
	sum := sha256.Sum256([]byte("crewlet/company-export/v1\x00" + id.String() + "\x00" + secret))
	return hex.EncodeToString(sum[:])
}

// admits reports whether secret is the export's, in constant time.
func admits(want string, id uuid.UUID, secret string) bool {
	got := verifier(id, secret)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func sealedFor(id uuid.UUID) string { return "company_export/" + id.String() }

func seal(c secrets.Cipher, id uuid.UUID, s sealed) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("companyexport: encode the recipient: %w", err)
	}
	out, err := c.Encrypt(string(raw), sealedFor(id))
	if err != nil {
		return "", fmt.Errorf("companyexport: seal the recipient: %w", err)
	}
	return out, nil
}

func open(c secrets.Cipher, id uuid.UUID, token string) (sealed, error) {
	raw, err := c.Decrypt(token, sealedFor(id))
	if err != nil {
		return sealed{}, fmt.Errorf("companyexport: open the recipient: %w", err)
	}
	var s sealed
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return sealed{}, fmt.Errorf("companyexport: read the recipient: %w", err)
	}
	return s, nil
}

// Link is the export's link on the engine's external address.
func Link(externalURL string, id uuid.UUID, secret string) string {
	return strings.TrimSuffix(externalURL, "/") + LinkRoute + id.String() + "." + secret
}
