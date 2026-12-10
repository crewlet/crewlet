// Package helped hands its requests to a term's helper, or to a runner of
// one, and once to a function that only looks like a runner.
package helped

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

func Ask(ctx context.Context, js jetstream.JetStream, t jsprovision.Timing) {
	_, _ = jsprovision.Read(ctx, func(ctx context.Context) (jetstream.Stream, error) {
		return js.Stream(ctx, "s")
	}, nil)
	_, _ = jsprovision.Read[int](ctx, func(ctx context.Context) (int, error) {
		return js.AccountInfo(ctx)
	}, func(int) {
		_, _ = js.AccountInfo(ctx) // want jetstream.JetStream.AccountInfo
	})
	_ = t.Ask(ctx, func(ctx context.Context) error { return js.DeleteStream(ctx, "s") }, nil)
	_ = askOnce(ctx, t, func(ctx context.Context) error { return js.DeleteStream(ctx, "s") })
	_ = viaRunner(ctx, t, func(ctx context.Context) error { return js.DeleteStream(ctx, "s") })
	_ = notARunner(ctx, t, func(ctx context.Context) error {
		return js.DeleteStream(ctx, "s") // want jetstream.StreamManager.DeleteStream
	})
	read := func(ctx context.Context) (int, error) {
		return js.AccountInfo(ctx) // want jetstream.JetStream.AccountInfo
	}
	_, _ = jsprovision.Read(ctx, read, nil)
}

// askOnce is a runner: its parameter goes to the helper and nowhere else.
func askOnce(ctx context.Context, t jsprovision.Timing, one func(context.Context) error) error {
	return t.Ask(ctx, one, nil)
}

// viaRunner is a runner through another.
func viaRunner(ctx context.Context, t jsprovision.Timing, one func(context.Context) error) error {
	return askOnce(ctx, t, one)
}

// notARunner also calls its parameter itself, with no term.
func notARunner(ctx context.Context, t jsprovision.Timing, one func(context.Context) error) error {
	if err := one(ctx); err != nil {
		return err
	}
	return t.Ask(ctx, one, nil)
}
