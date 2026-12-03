package platformmail

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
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

// TemplateInvitation is an invitation's link, sent to the person invited.
const TemplateInvitation Template = "invitation"

// Valid reports whether the hook takes t.
func (t Template) Valid() bool { return t == TemplateInvitation }

// The invitation template's fields.
const (
	FieldCompanyName = "company_name"
	FieldInviterName = "inviter_name"
	FieldLink        = "link"
	FieldExpiresAt   = "expires_at"
)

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
}

// Mail builds the invitation's mail, refusing (ErrRefused) what the hook
// would: now is the clock the expiry is judged against.
func (i Invitation) Mail(now time.Time) (Mail, error) {
	m := Mail{IdempotencyKey: "inv-" + i.ID, Template: TemplateInvitation, To: i.To,
		Fields: map[string]string{
			FieldCompanyName: strings.TrimSpace(i.CompanyName),
			FieldInviterName: strings.TrimSpace(i.InviterName),
			FieldLink:        i.Link,
			FieldExpiresAt:   i.ExpiresAt.UTC().Truncate(time.Second).Format(time.RFC3339),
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
	if err := checkAddress(m.To); err != nil {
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

// checkAddress takes one bare address, as the hook does.
func checkAddress(to string) error {
	if to == "" || len(to) > maxAddressBytes {
		return fmt.Errorf("%w: the address must be one address of at most %d characters", ErrRefused, maxAddressBytes)
	}
	a, err := mail.ParseAddress(to)
	if err != nil || a.Name != "" || a.Address != to {
		return fmt.Errorf("%w: the address must be a bare address such as name@example.com", ErrRefused)
	}
	return nil
}

// plainText is a name a mail client cannot render as markup or a link, with
// no invisible character that reorders it.
func plainText(v string, _ time.Time) error {
	n := utf8.RuneCountInString(v)
	switch {
	case !utf8.ValidString(v):
		return errors.New("is not UTF-8")
	case n == 0 || n > maxNameRunes:
		return fmt.Errorf("must be 1 to %d characters", maxNameRunes)
	case strings.TrimSpace(v) != v:
		return errors.New("has a leading or trailing space")
	case strings.ContainsAny(v, "<>"):
		return errors.New("holds < or >")
	case strings.Contains(v, "://"):
		return errors.New("holds a URL")
	}
	for _, r := range v {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return fmt.Errorf("holds the control or formatting character %U", r)
		}
	}
	return nil
}

// httpsLink is a link the hook takes: https on the default port, with no
// user information. Its host is api.external_url's by construction: where
// people reach this engine, and so where a hook expects its links to point.
func httpsLink(v string, _ time.Time) error {
	if len(v) > maxLinkBytes {
		return fmt.Errorf("is longer than %d characters", maxLinkBytes)
	}
	if strings.ContainsAny(v, "\\ \t\r\n") {
		return errors.New("holds a space or a backslash")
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
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(wire{Version: Version, IdempotencyKey: m.IdempotencyKey, Template: m.Template,
		To: m.To, Fields: m.Fields}); err != nil {
		return nil, fmt.Errorf("platformmail: encode the mail: %w", err)
	}
	body := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(body) > MaxBodyBytes {
		return nil, fmt.Errorf("%w: the body is %d bytes, over %d", ErrRefused, len(body), MaxBodyBytes)
	}
	return body, nil
}
