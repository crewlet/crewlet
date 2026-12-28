package webhooks

import (
	"github.com/crewlet/crewlet/internal/api/httpjson"

	"encoding/json"
	"net/http"
)

// MaxBodyBytes bounds what an unverified caller can make this process buffer.
//
// The body is read BEFORE the signature can be checked, so without a bound
// anyone who can reach the port picks the allocation size. 25 MiB is GitHub's
// documented ceiling, the largest of the six providers'.
//
// It is NOT the transport's limit: the wire cost depends on the BYTES (the
// event carries the re-marshaled body AND the signed bytes as base64, and
// encoding/json escapes '<', '>' and '&' to six bytes: 7.3x for ampersands,
// 2.3x for plain text), so no single divisor is right. An event that does not
// fit is refused with queue.ErrTooLarge, which Receiver.accept turns into 413.
const MaxBodyBytes = 25 << 20

// errBodyTooLarge is what a body over the cap surfaces as.
var errBodyTooLarge = httpjson.ErrTooLarge

// readBody reads at most MaxBodyBytes. The draining rule it relies on — an
// answer without a drained body reaches the provider as a connection reset
// rather than the status it was sent — lives with [httpjson.ReadBody].
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return httpjson.ReadBody(w, r, MaxBodyBytes)
}

// parseObject decodes a webhook body, accepting only a JSON object.
//
// json.Unmarshal happily produces a slice or a scalar, and every reader here
// immediately asks it for a field. A correctly signed list body must be a 400,
// not a panic on the way to a 500.
func parseObject(raw []byte) (map[string]any, bool) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, false
	}
	// A literal `null` unmarshals into a nil map with no error, which every
	// accessor below then reads as an empty object — a delivery with no
	// content at all, reported as accepted.
	if body == nil {
		return nil, false
	}
	return body, true
}

// The accessors. A webhook body is the only input in this package with no
// schema, so every read states what it does with a value of the wrong shape
// rather than asserting.

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func object(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}

// firstOf returns the first key that holds a non-empty string.
//
// Confluence names its event three different ways depending on the deployment
// and the era, and a reader that knew one of them would file every delivery
// from the others under "unknown".
func firstOf(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := str(m, k); v != "" {
			return v
		}
	}
	return ""
}
