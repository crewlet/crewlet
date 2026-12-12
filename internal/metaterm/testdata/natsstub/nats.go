// Package nats stands in for the client's legacy API: the declaring types and
// methods the gate's class names, and one of each kind it does not.
package nats

type Msg struct{}

type ConsumerInfo struct{}

type Subscription struct{}

func (s *Subscription) ConsumerInfo() (*ConsumerInfo, error) { return nil, nil }

func (s *Subscription) Unsubscribe() error { return nil }

type JetStream interface {
	Publish(subj string, data []byte) error
	Subscribe(subj string, cb func(*Msg)) (*Subscription, error)
}

type JetStreamManager interface {
	AddStream(name string) error
	GetMsg(name string, seq uint64) (*Msg, error)
}

type JetStreamContext interface {
	JetStream
	JetStreamManager
}
