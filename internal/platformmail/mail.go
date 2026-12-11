package platformmail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Version is the wire contract's version, the body's `version`.
const Version = 1

// Template is a mail the hook renders, by the name the wire contract gives it.
type Template string

// The templates.
const (
	// TemplateInvitation is an invitation's link, sent to the person invited.
	TemplateInvitation Template = "invitation"
	// TemplateExportReady is a company export's link, sent to the person who
	// asked for it once its archive is ready.
	TemplateExportReady Template = "export_ready"
)

// Valid reports whether the hook takes t.
func (t Template) Valid() bool { _, ok := templates[t]; return ok }

// The invitation template's fields.
const (
	FieldCompanyName = "company_name"
	FieldInviterName = "inviter_name"
	FieldLink        = "link"
	FieldExpiresAt   = "expires_at"
	FieldRole        = "role"
)

// FieldSizeBytes is the export_ready template's own field, beside
// company_name, link and expires_at.
const FieldSizeBytes = "size_bytes"

// Role is what an invitation makes the person invited, as its mail says it.
type Role string

// The roles an invitation confers: an administrator holds the `admin` grant,
// and a member holds only apps.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Valid reports whether the hook takes r.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleMember }

// The wire contract's bounds.
const (
	// MaxBodyBytes is the largest body the hook takes.
	MaxBodyBytes = 16 << 10
	// maxNameRunes bounds a plain-text field, maxLinkBytes a link and
	// maxAddressBytes the recipient.
	maxNameRunes    = 100
	maxLinkBytes    = 2048
	maxAddressBytes = 254
	// MaxExpiryAhead is the furthest ahead an expiry may lie.
	MaxExpiryAhead = 30 * 24 * time.Hour
)

// ErrRefused is a mail the hook would refuse, found before it is queued: a
// field outside the template's rules. Every refusal wraps it.
var ErrRefused = errors.New("platformmail: the hook would refuse this mail")

// Mail is one mail as the hook takes it: a template's name and its fields,
// never markup, a subject or a body of the engine's.
type Mail struct {
	// IdempotencyKey is picked once per mail and sent on every attempt.
	IdempotencyKey string            `json:"idempotency_key"`
	Template       Template          `json:"template"`
	To             string            `json:"to"`
	Fields         map[string]string `json:"fields"`
}

// idempotencyKey is the wire contract's key grammar, compiled at first use.
var idempotencyKey = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`) })

// Invitation is an invitation's mail as the engine knows it.
type Invitation struct {
	// ID is the invitation's id: its mail's idempotency key is derived
	// from it, so a retried issue of one invitation is one mail.
	ID string
	// To is the address it was issued for.
	To string
	// CompanyName and InviterName are display names, plain text.
	CompanyName string
	InviterName string
	// Link is the invitation's link, built on api.external_url.
	Link string
	// ExpiresAt is when the link stops working.
	ExpiresAt time.Time
	// Role is what redeeming it makes the person.
	Role Role
}

// InvitationKey is the idempotency key of invitation id's mail.
func InvitationKey(id string) string { return "inv-" + id }

// Mail builds the invitation's mail, refusing (ErrRefused) what the hook
// would: now is the clock the expiry is judged against.
func (i Invitation) Mail(now time.Time) (Mail, error) {
	m := Mail{IdempotencyKey: InvitationKey(i.ID), Template: TemplateInvitation, To: i.To,
		Fields: map[string]string{
			FieldCompanyName: strings.TrimSpace(i.CompanyName),
			FieldInviterName: strings.TrimSpace(i.InviterName),
			FieldLink:        i.Link,
			FieldExpiresAt:   i.ExpiresAt.UTC().Truncate(time.Second).Format(time.RFC3339),
			FieldRole:        string(i.Role),
		}}
	if err := m.Check(now); err != nil {
		return Mail{}, err
	}
	return m, nil
}

// ExportReady is a ready company export's mail as the engine knows it.
type ExportReady struct {
	// ID is the export's id: its mail's idempotency key is derived from it.
	ID string
	// To is the address of the person who asked for it.
	To string
	// CompanyName is the company's display name, plain text.
	CompanyName string
	// Link is the export's link, built on api.external_url.
	Link string
	// ExpiresAt is when the link stops working.
	ExpiresAt time.Time
	// SizeBytes is the archive's size.
	SizeBytes int64
}

// ExportReadyKey is the idempotency key of export id's mail.
func ExportReadyKey(id string) string { return "exp-" + id }

// Mail builds the export's mail, refusing (ErrRefused) what the hook would.
func (e ExportReady) Mail(now time.Time) (Mail, error) {
	m := Mail{IdempotencyKey: ExportReadyKey(e.ID), Template: TemplateExportReady, To: e.To,
		Fields: map[string]string{
			FieldCompanyName: strings.TrimSpace(e.CompanyName),
			FieldLink:        e.Link,
			FieldExpiresAt:   e.ExpiresAt.UTC().Truncate(time.Second).Format(time.RFC3339),
			FieldSizeBytes:   strconv.FormatInt(e.SizeBytes, 10),
		}}
	if err := m.Check(now); err != nil {
		return Mail{}, err
	}
	return m, nil
}

// field is one field a template declares, and its rule.
type field struct {
	name     string
	required bool
	check    func(v string, now time.Time) error
}

// templates is each template's fields: exactly these are sent.
var templates = map[Template][]field{
	TemplateInvitation: {
		{name: FieldCompanyName, required: true, check: plainText},
		{name: FieldInviterName, required: true, check: plainText},
		{name: FieldLink, required: true, check: httpsLink},
		{name: FieldExpiresAt, check: expiry},
		{name: FieldRole, required: true, check: role},
	},
	TemplateExportReady: {
		{name: FieldCompanyName, required: true, check: plainText},
		{name: FieldLink, required: true, check: httpsLink},
		{name: FieldExpiresAt, required: true, check: expiry},
		{name: FieldSizeBytes, required: true, check: byteCount},
	},
}

// Check refuses (ErrRefused) a mail the hook would: a key, address or
// template it does not take, a field the template does not declare, a
// required one missing, or a field outside its rule.
func (m Mail) Check(now time.Time) error {
	if !idempotencyKey().MatchString(m.IdempotencyKey) {
		return fmt.Errorf("%w: the idempotency key %q is not 1 to 128 characters of A-Z a-z 0-9 . _ : -",
			ErrRefused, m.IdempotencyKey)
	}
	if err := CheckAddress(m.To); err != nil {
		return err
	}
	fields, ok := templates[m.Template]
	if !ok {
		return fmt.Errorf("%w: no template %q", ErrRefused, m.Template)
	}
	for name := range m.Fields {
		if !declares(fields, name) {
			return fmt.Errorf("%w: template %s has no field %q", ErrRefused, m.Template, name)
		}
	}
	for _, f := range fields {
		v, ok := m.Fields[f.name]
		switch {
		case !ok && f.required:
			return fmt.Errorf("%w: field %s is required", ErrRefused, f.name)
		case !ok:
			continue
		}
		if err := f.check(v, now); err != nil {
			return fmt.Errorf("%w: field %s %w", ErrRefused, f.name, err)
		}
	}
	return nil
}

func declares(fields []field, name string) bool {
	for _, f := range fields {
		if f.name == name {
			return true
		}
	}
	return false
}

// CheckAddress refuses (ErrRefused) an address the hook would: one bare
// address in printable ASCII, as the hook takes it; net/mail alone passes
// characters that change how an address is shown (U+0085, U+2028, U+202E).
func CheckAddress(to string) error {
	if to == "" || len(to) > maxAddressBytes {
		return fmt.Errorf("%w: the address must be one address of at most %d bytes", ErrRefused, maxAddressBytes)
	}
	for i := range len(to) {
		if to[i] <= ' ' || to[i] > '~' {
			return fmt.Errorf("%w: the address must be printable ASCII without spaces", ErrRefused)
		}
	}
	a, err := mail.ParseAddress(to)
	if err != nil || a.Name != "" || a.Address != to {
		return fmt.Errorf("%w: the address must be a bare address such as name@example.com", ErrRefused)
	}
	return nil
}

// linkDots are the separators IDNA maps to a full stop, which a mail client
// may link like one.
const linkDots = `.\x{3002}\x{FF0E}\x{FF61}`

// domainLike is a token a mail client may turn into a link: "www." or a dot
// between a letter or digit and two more, as in "example.com". "Acme Inc." and
// "J. R. R. Tolkien" are not. Compiled at first use.
var domainLike = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)www[` + linkDots + `]|[\p{L}\p{N}][` + linkDots + `][\p{L}\p{N}]{2}`)
})

// plainText is a name a mail client cannot render as markup or turn into a
// link, made only of letters, marks, numbers, punctuation, symbols and spaces.
func plainText(v string, _ time.Time) error {
	n := utf8.RuneCountInString(v)
	switch {
	case !utf8.ValidString(v):
		return errors.New("is not UTF-8")
	case n == 0 || n > maxNameRunes:
		return fmt.Errorf("must be 1 to %d characters", maxNameRunes)
	case strings.TrimSpace(v) != v:
		return errors.New("has a leading or trailing space")
	case strings.ContainsAny(v, "<>@"):
		return errors.New("holds <, > or @")
	case strings.Contains(v, "://"), domainLike().MatchString(v):
		return errors.New("holds a URL, an address or a domain")
	}
	for _, r := range v {
		if !plainRune(r) {
			return fmt.Errorf("holds the character %U", r)
		}
	}
	return nil
}

// plainRune refuses control, format, private use, surrogate and unassigned
// code points, and line and paragraph separators.
func plainRune(r rune) bool {
	if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp) {
		return false
	}
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs)
}

// httpsLink is a link the hook takes: https on the default port, with no
// user information. Its host is api.external_url's by construction: where
// people reach this engine, and so where a hook expects its links to point.
func httpsLink(v string, _ time.Time) error {
	if len(v) > maxLinkBytes {
		return fmt.Errorf("is longer than %d bytes", maxLinkBytes)
	}
	for i := range len(v) {
		if !uriByte(v[i]) {
			return errors.New("holds a character a URI may not (RFC 3986)")
		}
	}
	u, err := url.Parse(v)
	switch {
	case err != nil:
		return errors.New("is not a URL")
	case u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "":
		return errors.New("must be an https URL without user information")
	case u.Port() != "" && u.Port() != "443":
		return errors.New("must not name a port other than 443")
	}
	return nil
}

// uriByte is what RFC 3986 allows in a URI: unreserved, reserved, and "%".
func uriByte(b byte) bool {
	switch {
	case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		return true
	}
	return strings.IndexByte("-._~:/?#[]@!$&'()*+,;=%", b) >= 0
}

// expiry is an RFC 3339 instant in UTC, ahead of now by at most
// [MaxExpiryAhead].
func expiry(v string, now time.Time) error {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil || !strings.HasSuffix(v, "Z") {
		return errors.New("must be an RFC 3339 time in UTC")
	}
	if !t.After(now) || t.Sub(now) > MaxExpiryAhead {
		return fmt.Errorf("must be in the future and at most %s ahead", MaxExpiryAhead)
	}
	return nil
}

// byteCount is a size in bytes: decimal digits, no sign or leading zero.
func byteCount(v string, _ time.Time) error {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != v {
		return errors.New("must be a whole number of bytes in decimal")
	}
	return nil
}

// role is one of the roles an invitation confers.
func role(v string, _ time.Time) error {
	if !Role(v).Valid() {
		return fmt.Errorf("must be %s or %s", RoleAdmin, RoleMember)
	}
	return nil
}

// wire is the body's shape, members in the contract's order.
type wire struct {
	Version        int               `json:"version"`
	IdempotencyKey string            `json:"idempotency_key"`
	Template       Template          `json:"template"`
	To             string            `json:"to"`
	Fields         map[string]string `json:"fields"`
}

// Body is the request body the hook takes for m: the exact bytes signed and
// sent, never re-encoded after signing.
func (m Mail) Body() ([]byte, error) {
	body, err := compact(wire{Version: Version, IdempotencyKey: m.IdempotencyKey, Template: m.Template,
		To: m.To, Fields: m.Fields})
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBodyBytes {
		return nil, fmt.Errorf("%w: the body is %d bytes, over %d", ErrRefused, len(body), MaxBodyBytes)
	}
	return body, nil
}

// compact is v's JSON with nothing escaped that JSON does not require: an
// ampersand escaped as markup is six bytes, which would put the widest mail a
// template allows past the hook's body and the queue's record.
func compact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("platformmail: encode the mail: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
