package bare

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

// A test's request is bounded by its test: not counted.
func TestNothing(t *testing.T) {
	var js jetstream.JetStream
	if js != nil {
		_, _ = js.Stream(context.Background(), "s")
	}
}
