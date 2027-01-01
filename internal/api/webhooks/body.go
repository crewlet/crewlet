package webhooks

import (
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/queue"
)

// MaxBodyBytes bounds what an unverified caller can make this process buffer:
// 4,718,016 bytes, about 4.5 MiB.
//
// The body is read BEFORE the signature can be checked, so without a bound
// anyone who can reach the port picks the allocation size.
//
// IT IS WHAT THE INBOUND MAILBOX CAN TAKE: the event carries the body once, as
// base64, which is four bytes for every three whatever they are, so a longer one
// could never be queued. One whose headers leave it no room is refused with queue.ErrTooLarge,
// which Receiver.accept turns into 413.
const MaxBodyBytes = queue.MaxInboundBytes / 4 * 3

// errBodyTooLarge is what a body over the cap surfaces as.
var errBodyTooLarge = httpjson.ErrTooLarge

// readBody reads at most MaxBodyBytes. The draining rule it relies on — an
// answer without a drained body reaches the provider as a connection reset
// rather than the status it was sent — lives with [httpjson.ReadBody].
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return httpjson.ReadBody(w, r, MaxBodyBytes)
}
