// Package jetstream stands in for the client's API: the declaring types and
// methods the gate's class names, and one of each kind it does not.
package jetstream

import "context"

type StreamManager interface {
	Stream(ctx context.Context, name string) (Stream, error)
	DeleteStream(ctx context.Context, name string) error
}

type StreamConsumerManager interface {
	CreateConsumer(ctx context.Context, stream string) (Consumer, error)
}

type KeyValueManager interface {
	KeyValue(ctx context.Context, bucket string) (KeyValue, error)
}

type JetStream interface {
	AccountInfo(ctx context.Context) (int, error)
	Publish(ctx context.Context, subj string, data []byte) error
	StreamManager
	StreamConsumerManager
	KeyValueManager
}

type ConsumerManager interface {
	Consumer(ctx context.Context, name string) (Consumer, error)
}

type Stream interface {
	ConsumerManager
	Info(ctx context.Context) (int, error)
	GetMsg(ctx context.Context, seq uint64) ([]byte, error)
}

type Consumer interface {
	Info(ctx context.Context) (int, error)
	Fetch(n int) error
}

type KeyValue interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Watch(ctx context.Context, keys string) (any, error)
	Status(ctx context.Context) (int, error)
}
