// Package marked names its bounds, rightly and wrongly.
package marked

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func Ask(ctx context.Context, js jetstream.JetStream) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, _ = js.Stream(ctx, "s") //metaterm:bound the minute above, a whole restore's
	//metaterm:bound the minute above, a whole restore's
	_, _ = js.Stream(ctx, "s")
	// want-refused
	//metaterm:bound
	_, _ = js.Stream(ctx, "s")
	// want-refused
	//metaterm:bound covers nothing

	// want-refused
	//metaterm:boundary is no marker
	_, _ = js.Stream(ctx, "s") // want jetstream.StreamManager.Stream
	//metaterm:bound the minute above, for the next line alone
	_, _ = js.Stream(ctx, "u")
	_, _ = js.Stream(ctx, "v") // want jetstream.StreamManager.Stream
	_, _ = js.Stream(ctx, "w") //metaterm:bound the minute above, for its own line alone
	_, _ = js.Stream(ctx, "x") // want jetstream.StreamManager.Stream
}
