package webpush

import (
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	// maxEndpointBytes bounds an address. The makers' own run from about 200
	// bytes (Google's, Apple's) to about 600 (Microsoft's, which carries a
	// token), and the standard gives no bound.
	maxEndpointBytes = 2048

	// authBytes is the length of the secret a browser makes with its key pair
	// (RFC 8291, section 3.2).
	authBytes = 16
)

// ErrInvalidSubscription is a subscription no browser makes, or one this engine
// will not send to.
var ErrInvalidSubscription = errors.New("webpush: not a push subscription")

// Subscription is where one browser takes messages, as its `PushSubscription`
// writes itself (`toJSON`): the address at its push service, its public key and
// its secret, both base64url. Whoever keeps one keeps it sealed: the three
// together identify a person's device.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"`
	Auth     string `json:"auth"`
}

// receiver is a checked subscription.
type receiver struct {
	url   *url.URL
	point *ecdh.PublicKey
	auth  []byte
}

// Check refuses a subscription this engine cannot or will not send to, naming
// the member that is wrong and never its value.
func (s Subscription) Check() error {
	_, err := s.receiver()
	return err
}

// Service is the origin of the push service, which is all a log, a metric or a
// screen may say of an address.
func (s Subscription) Service() string {
	to, err := s.receiver()
	if err != nil {
		return ""
	}
	return originOf(to.url)
}

// receiver reads and checks the three members.
func (s Subscription) receiver() (receiver, error) {
	at, err := endpointOf(s.Endpoint)
	if err != nil {
		return receiver{}, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(s.P256dh)
	if err != nil {
		return receiver{}, fmt.Errorf("%w: `p256dh` is not base64url", ErrInvalidSubscription)
	}
	// A POINT OFF THE CURVE WOULD GIVE THE ENGINE'S KEY AWAY (RFC 8291, section
	// 7): NewPublicKey refuses one.
	point, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return receiver{}, fmt.Errorf("%w: `p256dh` is not a P-256 public key", ErrInvalidSubscription)
	}
	auth, err := base64.RawURLEncoding.DecodeString(s.Auth)
	if err != nil || len(auth) != authBytes {
		return receiver{}, fmt.Errorf("%w: `auth` is not %d bytes of base64url", ErrInvalidSubscription, authBytes)
	}
	return receiver{url: at, point: point, auth: auth}, nil
}

// endpointOf reads an address: https on its own port, since every push service
// is there and a port is one more thing whoever named the address could aim.
func endpointOf(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > maxEndpointBytes {
		return nil, fmt.Errorf("%w: `endpoint` must be 1 to %d bytes", ErrInvalidSubscription, maxEndpointBytes)
	}
	at, err := url.Parse(raw)
	switch {
	// WITHOUT url.Parse's OWN ERROR, which quotes the address.
	case err != nil, at.Scheme != "https", at.Hostname() == "", at.User != nil, at.Fragment != "":
		return nil, fmt.Errorf("%w: `endpoint` must be an https address", ErrInvalidSubscription)
	case at.Port() != "" && at.Port() != "443":
		return nil, fmt.Errorf("%w: `endpoint` must be on https's own port", ErrInvalidSubscription)
	}
	return at, nil
}

// originOf is an address's origin as a token names it: lower case, and without
// the port, which is https's own.
func originOf(at *url.URL) string {
	return "https://" + strings.ToLower(strings.TrimSuffix(at.Host, ":443"))
}
