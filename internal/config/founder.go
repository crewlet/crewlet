package config

import (
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
)

// ---- api.auth.founder ------------------------------------------------------ //

// FounderSeed is the company's first person, seeded as an invitation to admin
// on a human seat whose link whatever runs this engine minted and delivers.
// Create-only: issued while nobody is enrolled, and never again once somebody
// is. Tier A holds the link's id and its secret's SHA-256, never the secret.
type FounderSeed struct {
	// Email is the address the invitation is for.
	Email string `yaml:"email,omitempty" json:"email,omitempty" js:"maxlen=320" desc:"The first person's email address. Their invitation is issued while nobody is enrolled in the company, and never once somebody is."`

	// Seat is the human seat the first person holds, by its handle.
	Seat string `yaml:"seat,omitempty" json:"seat,omitempty" desc:"Handle of the human seat in the company document the first person holds."`

	// InvitationID is the invitation's id, a UUIDv7 the link carries.
	InvitationID string `yaml:"invitation_id,omitempty" json:"invitation_id,omitempty" desc:"The invitation's id, a UUIDv7, as the link carries it: <api.external_url>/dashboard#/invite/<invitation_id>.<secret>."`

	// InvitationSHA256 is the lowercase hex SHA-256 of the link's secret.
	InvitationSHA256 string `yaml:"invitation_sha256,omitempty" json:"invitation_sha256,omitempty" js:"pattern=^[0-9a-f]{64}$" desc:"Lowercase hex SHA-256 of the invitation link's secret, which whatever runs the engine mints and delivers. The secret is never written here."`
}

// IsZero lets an unset block drop out of a JSON round trip.
func (f FounderSeed) IsZero() bool {
	return f.Email == "" && f.Seat == "" && f.InvitationID == "" && f.InvitationSHA256 == ""
}

func (f *FounderSeed) validate(path Path) error {
	var p problems
	if f.IsZero() {
		return nil
	}
	if f.Email == "" {
		p.add(at(path, "email"), ErrMissing, "required: the first person's email address")
	} else if parsed, err := mail.ParseAddress(f.Email); err != nil || parsed.Address != f.Email {
		p.add(at(path, "email"), ErrShape, "%q isn't a bare email address", f.Email)
	}
	if !iam.ValidSeatHandle(f.Seat) {
		p.add(at(path, "seat"), ErrShape, "%q isn't a seat handle. Name the human seat "+
			"the company document declares for the first person", f.Seat)
	}
	if id, err := uuid.Parse(f.InvitationID); err != nil || id.Version() != 7 ||
		id.String() != f.InvitationID {
		p.add(at(path, "invitation_id"), ErrShape,
			"isn't a lowercase UUIDv7. Mint one for the invitation link")
	}
	if !isSHA256Hex(f.InvitationSHA256) {
		p.add(at(path, "invitation_sha256"), ErrShape,
			"isn't a SHA-256 digest. Write the 64 lowercase hex characters "+
				"`printf '%%s' \"$SECRET\" | sha256sum` prints")
	}
	return p.err()
}

// isSHA256Hex reports whether a value is a SHA-256 digest in lowercase hex, the
// one form Tier A takes a digest in.
func isSHA256Hex(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && value == strings.ToLower(value)
}
