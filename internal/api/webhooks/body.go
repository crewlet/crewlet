package webhooks

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
)

// MaxBodyBytes bounds what an unverified caller can make this process buffer.
//
// The body is read BEFORE the signature can be checked, so without a bound
// anyone who can reach the port picks the allocation size. 25 MiB is GitHub's
// documented ceiling, the largest known of an app a module connects.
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
