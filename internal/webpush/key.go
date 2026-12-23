package webpush

import (
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/runtoken"
)

const (
	// serverKeyDomain and topicKeyDomain separate the two keys the company's
	// secret derives from each other and from every other use of it.
	serverKeyDomain = "crewlet/web-push/server/v1"
	topicKeyDomain  = "crewlet/web-push/topic/v1"

	// minSecretBytes is the least a secret may hold: 32 random bytes, which
	// base64 writes in 44.
	minSecretBytes = 32

	// tokenLife is how long a token is good for, and tokenRenew how much of it
	// may be left before the next message takes a new one. Twelve hours of the
	// day RFC 8292 allows, so a clock up to half a day off on either side is
	// still believed.
	tokenLife  = 12 * time.Hour
	tokenRenew = tokenLife / 2

	// topicBytes makes the longest topic a push service takes: 32 characters
	// of base64url (RFC 8030, section 5.4).
	topicBytes = 24
)

// Key is the company's own application server key (RFC 8292). Every subscription
// is made for its public half, and a push service takes a message for one only
// under the private half: a company that loses the key reaches no device until
// each has subscribed again.
type Key struct {
	private *ecdsa.PrivateKey
	public  string
	topics  []byte

	// tokens are the live ones by push service: signing is the same work for
	// one message as for the next thousand.
	mu     sync.Mutex
	tokens map[string]token
}

// token is a signed claim and when it ends.
type token struct {
	signed string
	until  time.Time
}

// NewKey is the key the company's secret derives.
func NewKey(secret string) (*Key, error) {
	if len(secret) < minSecretBytes {
		return nil, fmt.Errorf("webpush: the company's push secret is %d bytes, under the %d a key needs",
			len(secret), minSecretBytes)
	}
	private, err := es256.Derive(func(try int) []byte {
		return runtoken.DeriveKey(serverKeyDomain+"#"+strconv.Itoa(try), "", secret)
	})
	if err != nil {
		return nil, fmt.Errorf("webpush: the company's push secret: %w", err)
	}
	point, err := private.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("webpush: the company's push key: %w", err)
	}
	return &Key{
		private: private,
		public:  base64.RawURLEncoding.EncodeToString(point),
		topics:  runtoken.DeriveKey(topicKeyDomain, "", secret),
		tokens:  map[string]token{},
	}, nil
}

// Public is the key a browser subscribes with (`applicationServerKey`): the
// public point, uncompressed, in base64url.
func (k *Key) Public() string { return k.public }

// authorization is the header that says who is sending to a push service
// (RFC 8292, section 3): a token for that service alone, and the key it is
// signed with.
func (k *Key) authorization(service, contact string, now time.Time) (string, error) {
	if service == "" || contact == "" {
		return "", errors.New("webpush: a token names its push service and its contact")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	held, ok := k.tokens[service]
	if !ok || held.until.Sub(now) < tokenRenew || held.until.Sub(now) > tokenLife {
		until := now.Add(tokenLife)
		signed, err := es256.Sign(k.private, "", "JWT", map[string]any{
			"aud": service, "exp": until.Unix(), "sub": contact,
		})
		if err != nil {
			return "", fmt.Errorf("webpush: sign a token: %w", err)
		}
		// THE ENDED ONES GO AS A NEW ONE COMES, so the map holds only the
		// services written to in the last half day.
		for at, t := range k.tokens {
			if !t.until.After(now) {
				delete(k.tokens, at)
			}
		}
		held = token{signed: signed, until: until}
		k.tokens[service] = held
	}
	return "vapid t=" + held.signed + ", k=" + k.public, nil
}

// topic is what a push service is told a message is about: enough to replace
// one it still holds for this device by a later one, and nothing else.
func (k *Key) topic(endpoint, about string) string {
	mac := hmac.New(sha256.New, k.topics)
	mac.Write([]byte(endpoint + "\x00" + about))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:topicBytes])
}
