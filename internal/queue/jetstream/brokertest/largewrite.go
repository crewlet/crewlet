package brokertest

import (
	"context"
	"testing"
	"time"
)

// largeWriteFor only ends a hang. It is what queuetest gives a keep at the
// transport's ceiling (its keepFor): one took 7 s on a loaded runner under the
// race detector.
const largeWriteFor = 2 * time.Minute

// LargeWrite is t's context with a deadline of its own, for a write or a read of
// megabytes on a connection no link stands on. One that sets no deadline is held
// to jsapi.RequestTerm, five seconds sized for a raft commit, so on a loaded
// runner a case about a size would fail on time. Across a link the backend
// adds the crossing itself, and a case needs none.
func LargeWrite(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), largeWriteFor)
	t.Cleanup(cancel)
	return ctx
}
