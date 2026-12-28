package mailout

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx"
)

// THE ROAD DIALS THROUGH THE GUARD where nobody hands it a Dial of his own, and to the port of a
// mail server. A stranger's domain names the address, and the answer of the DNS may be out of
// date by then, or this very machine.
func TestTheRoadDialsThroughTheGuard(t *testing.T) {
	t.Parallel()
	conn, err := new(Road).dial(t.Context(), "127.0.0.1")
	if conn != nil || !errors.Is(err, httpx.ErrNotPublic) || !strings.Contains(err.Error(), " 127.0.0.1:25: ") {
		t.Errorf("the dial of an address of this machine gives %v, %v", conn, err)
	}
}
