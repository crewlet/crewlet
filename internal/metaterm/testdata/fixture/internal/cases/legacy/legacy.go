// Package legacy asks through the client's legacy context.
package legacy

import "github.com/nats-io/nats.go"

func Ask(js nats.JetStreamContext) {
	sub, _ := js.Subscribe("s", func(*nats.Msg) {}) // want nats.JetStream.Subscribe
	_, _ = sub.ConsumerInfo()                       // want nats.Subscription.ConsumerInfo
	_ = sub.Unsubscribe()
	_ = js.AddStream("s") // want nats.JetStreamManager.AddStream
	_, _ = js.GetMsg("s", 1)
	_ = js.Publish("s", nil)
}
