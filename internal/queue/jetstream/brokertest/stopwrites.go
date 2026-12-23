package brokertest

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// StopWrites brings the broker with its store under storeDir to refuse every write to
// stream from now on, on a disk that is well again: its message files can't be made
// while api fills it through subject, one of stream's, until stopped says so of the
// last write's error, and can be once this returns. Only starting that broker again
// ends it.
func StopWrites(t testing.TB, api jetstream.JetStream, storeDir, stream, subject string, stopped func(error) bool) {
	t.Helper()
	mend := Unopenable(t, storeDir, stream)
	defer mend()
	// A new file is due every few MiB, so this passes several.
	const chunk, most = 512 << 10, 64
	for range most {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		_, err := api.Publish(ctx, subject, make([]byte, chunk))
		cancel()
		if stopped(err) {
			return
		}
	}
	t.Fatalf("brokertest: %d MiB later the broker still writes %s", most*chunk>>20, stream)
}
