package brokertest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// StopWrites brings the broker with its store under storeDir to refuse every write to
// stream from now on, on a disk that is well again: its message files can't be made
// while api fills it through subject, one of stream's, until a write goes unanswered,
// and can be once this returns. Only starting that broker again ends it.
//
// FOR A STREAM OF ONE COPY. One of several may go on without a write unanswered: where the
// failing member's own snapshot meets the closed files, another leads before the next write.
func StopWrites(t testing.TB, api jetstream.JetStream, storeDir, stream, subject string) {
	t.Helper()
	mend := Unopenable(t, storeDir, stream)
	defer mend()
	// A new file is due every few MiB, so this passes several.
	const chunk, most = 512 << 10, 64
	for range most {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		_, err := api.Publish(ctx, subject, make([]byte, chunk))
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return
		}
	}
	t.Fatalf("brokertest: %d MiB later the broker still writes %s", most*chunk>>20, stream)
}
