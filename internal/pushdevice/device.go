package pushdevice

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/webpush"
)

// maxAgentBytes is the most of a browser's User-Agent a device keeps, as a
// session keeps it (iamdomain.MaxSessionUserAgent): past the longest a browser
// sends.
const maxAgentBytes = 512

// Caller is who a browser speaks for: the person signed in on it, and what their
// session's bearer states, which is what ends the device with it.
type Caller struct {
	Person  uuid.UUID
	Session coord.PushSession
	// Proved is a proof of who they are fresh enough to add a device on.
	Proved bool
}

// Stated is what a browser says of itself.
type Stated struct {
	Subscription webpush.Subscription
	// ServerKey is the company's public key it subscribed under.
	ServerKey string
	// Agent is its User-Agent, which names it in its person's list.
	Agent string
	// Groups are what it is told.
	Groups []personpush.Group
}

// check refuses a statement no dashboard makes.
func (s Stated) check() error {
	if err := s.Subscription.Check(); err != nil {
		return err
	}
	if len(s.Groups) == 0 {
		return fmt.Errorf("%w: it names no group to be told of", ErrInvalid)
	}
	for i, group := range s.Groups {
		if !group.Valid() || slices.Contains(s.Groups[:i], group) {
			return fmt.Errorf("%w: its groups must be among this engine's, each once", ErrInvalid)
		}
	}
	return nil
}

// groups is s's groups as a record names them.
func (s Stated) groups() []string {
	out := make([]string, 0, len(s.Groups))
	for _, group := range s.Groups {
		out = append(out, string(group))
	}
	return out
}

// Device is one browser as its person's list shows it.
type Device struct {
	ID string
	// Agent is its User-Agent, and Service the origin of its push service; both
	// are empty where this node cannot open the record.
	Agent   string `untrusted:"name"`
	Service string
	Groups  []personpush.Group
	// AddedAt is when it was turned on, SeenAt when its browser last said so.
	AddedAt time.Time
	SeenAt  time.Time
}

// ErrInvalid is a statement no dashboard makes.
var ErrInvalid = errors.New("pushdevice: not a device's statement")

// idOf names the browser that takes messages at endpoint.
func idOf(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

// isID reports whether id is one [idOf] could have made, so that nothing else
// is ever asked of the register.
func isID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == sha256.Size
}

// address is what a record keeps sealed: where the browser takes messages, and
// what it says it is.
type address struct {
	Subscription webpush.Subscription `json:"subscription"`
	Agent        string               `json:"agent,omitempty"`
}

// sealedFor binds a sealed address to its device and person, so one moved to
// another record opens on none.
func sealedFor(id, person string) string { return "push_device/" + id + "/" + person }

// seal is a statement's address under the keyring's active key.
func seal(cipher secrets.Cipher, id, person string, s Stated) (string, error) {
	agent := strings.ToValidUTF8(strings.TrimSpace(s.Agent), "")
	raw, err := plainjson.Marshal(address{Subscription: s.Subscription, Agent: textcut.Bytes(agent, maxAgentBytes)}, "")
	if err != nil {
		return "", fmt.Errorf("pushdevice: encode a device's address: %w", err)
	}
	sealed, err := cipher.Encrypt(string(raw), sealedFor(id, person))
	if err != nil {
		return "", fmt.Errorf("pushdevice: seal a device's address: %w", err)
	}
	return sealed, nil
}

// open reads a record's address.
func open(cipher secrets.Cipher, rec coord.PushDevice) (address, error) {
	raw, err := cipher.Decrypt(rec.Sealed, sealedFor(rec.ID, rec.Person))
	if err != nil {
		return address{}, fmt.Errorf("pushdevice: open device %s: %w", rec.ID, err)
	}
	var out address
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return address{}, fmt.Errorf("pushdevice: device %s does not hold an address", rec.ID)
	}
	return out, nil
}
