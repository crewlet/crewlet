// Package casestest is test support, by its name: not counted.
package casestest

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func Ask(ctx context.Context, js jetstream.JetStream) { _, _ = js.Stream(ctx, "s") }
