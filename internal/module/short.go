package module

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/crewlet/crewlet/internal/org"
)

// How much of an agent's handle its short name has, and how many digits of the handle's hash.
// With them a name such as `crewlet-<company>-seat-<short>` stays inside the 61 characters
// that AWS holds a certificate's name to, for a company's name of 20.
const (
	shortHandle = 20
	shortHash   = 6
)

// Short is an agent's name at a vendor that allows few characters: the front of its handle,
// and the start of the handle's hash. THE HASH KEEPS APART two handles that begin alike:
// where a vendor trusts a name, two agents with one could each become the other.
func Short(handle string) string {
	handle = strings.TrimSpace(handle)
	head := org.Slugify(handle)
	if len(head) > shortHandle {
		head = strings.TrimRight(head[:shortHandle], "-")
	}
	if head == "" {
		head = "agent"
	}
	sum := sha256.Sum256([]byte(handle))
	return head + "-" + hex.EncodeToString(sum[:])[:shortHash]
}
