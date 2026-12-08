package config

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// ---- platform mail ---------------------------------------------------------- //

// PlatformMail is the mail hook this node hands the engine's own mail to
// (ADR-0189, internal/platformmail): an invitation's link, sent to the person
// invited, by a service the operator runs. Unset is off: the engine sends no
// mail, and every link is shown to the person who made it. Tier A because the
// key is the node's credential at the hook.
type PlatformMail struct {
	// URL is the hook's mail route.
	URL string `yaml:"url,omitempty" json:"url,omitempty" js:"maxlen=2048" desc:"The mail hook's mail route, an http or https URL (http://mail-hook.example.internal/v1/mail). Each request carries a link that signs a person in, so plain http belongs only on a network nobody else can read. Unset turns platform mail off."`

	// KeyID names the key at the hook.
	KeyID string `yaml:"key_id,omitempty" json:"key_id,omitempty" js:"pattern=^[a-z0-9]{16,64}$" desc:"The id the hook knows key by: 16 to 64 lowercase letters and digits. Required with url."`

	// Key is the signing key, base64.
	Key string `secret:"true" yaml:"key,omitempty" json:"key,omitempty" desc:"The key every request is signed with (HMAC-SHA256): 32 to 64 bytes, standard base64, or a ${VAR} reference to it. Required with url."`
}

// The key's size range, in decoded bytes, and the URL's longest.
const (
	minPlatformMailKeyBytes = 32
	maxPlatformMailKeyBytes = 64
	maxPlatformMailURLBytes = 2048
)

// platformMailKeyID is the hook's key id grammar, compiled at first use.
var platformMailKeyID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9]{16,64}$`) })

// IsZero lets an unset block drop out of a JSON round trip.
func (m PlatformMail) IsZero() bool { return m.URL == "" && m.KeyID == "" && m.Key == "" }

// On reports whether this node hands mail to a hook.
func (m PlatformMail) On() bool { return strings.TrimSpace(m.URL) != "" }

// SigningKey is the decoded key, valid once the block validated.
func (m PlatformMail) SigningKey() ([]byte, error) {
	return base64.StdEncoding.DecodeString(strings.TrimSpace(m.Key))
}

func (m *PlatformMail) validate(path Path, externalURL string) error {
	var p problems
	if !m.On() {
		if m.KeyID != "" || m.Key != "" {
			p.add(at(path, "url"), ErrMissing,
				"key_id and key are set but url is not: set the hook's url, or remove the block")
		}
		return p.err()
	}
	if problem := platformMailURLProblem(m.URL); problem != "" {
		p.add(at(path, "url"), ErrShape, "%s", problem)
	}
	if !platformMailKeyID().MatchString(m.KeyID) {
		p.add(at(path, "key_id"), ErrShape, "must be 16 to 64 lowercase letters and digits, the id the hook knows the key by")
	}
	switch key, err := m.SigningKey(); {
	case strings.TrimSpace(m.Key) == "":
		p.add(at(path, "key"), ErrMissing, "required with url: the key every request is signed with")
	case err != nil:
		p.add(at(path, "key"), ErrShape, "is not standard base64")
	case len(key) < minPlatformMailKeyBytes || len(key) > maxPlatformMailKeyBytes:
		p.add(at(path, "key"), ErrOutOfRange, "decodes to %d bytes; the hook takes %d to %d",
			len(key), minPlatformMailKeyBytes, maxPlatformMailKeyBytes)
	}
	// THE LINKS A MAIL CARRIES ARE BUILT ON api.external_url, and the hook
	// takes only an https link on the default port: anything else is a mail
	// refused at every attempt, so it is refused here, once.
	if base := strings.TrimSpace(externalURL); base != "" {
		if u, err := url.Parse(base); err == nil && (u.Scheme != "https" || (u.Port() != "" && u.Port() != "443")) {
			p.add(field("api.external_url"), ErrConflict,
				"is %q, and platform_mail sends links built on it: the mail hook takes only https links "+
					"on the default port. Serve the dashboard over https, or remove platform_mail", base)
		}
	}
	return p.err()
}

// platformMailURLProblem says what is wrong with a hook URL, "" for nothing.
func platformMailURLProblem(raw string) string {
	if len(raw) > maxPlatformMailURLBytes {
		return "is longer than 2048 characters"
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return "must be an absolute http or https URL, such as http://mail-hook.example.internal/v1/mail"
	case u.User != nil:
		return "must not carry user information: the request is signed with key"
	case u.RawQuery != "" || u.Fragment != "":
		return "must not carry a query or a fragment"
	}
	return ""
}
