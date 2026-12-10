// Package bare asks the broker with no term the gate can see.
package bare

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// held embeds a bucket, so its Watch is the bucket's own.
type held struct{ jetstream.KeyValue }

func Ask(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue, api jsapi.API) {
	st, _ := js.Stream(ctx, "s") // want jetstream.StreamManager.Stream
	_, _ = st.Info(ctx)          // want jetstream.Stream.Info
	_, _ = st.GetMsg(ctx, 1)
	_ = js.Publish(ctx, "s", nil)
	_, _ = js.AccountInfo(ctx)          // want jetstream.JetStream.AccountInfo
	c, _ := js.CreateConsumer(ctx, "s") // want jetstream.StreamConsumerManager.CreateConsumer
	_, _ = c.Info(ctx)                  // want jetstream.Consumer.Info
	_ = c.Fetch(1)
	_, _ = kv.Get(ctx, "k")
	_, _ = held{kv}.Watch(ctx, ">") // want jetstream.KeyValue.Watch
	status := kv.Status             // want jetstream.KeyValue.Status
	_, _ = status(ctx)
	_, _ = api.Subject("$JS.API.STREAM.PURGE.s") // want jsapi.API.Subject
	_ = api.Named()
	go func() {
		_ = js.DeleteStream(ctx, "s") // want jetstream.StreamManager.DeleteStream
	}()
}
