package jsapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
)

// owner is the process a client speaks for, as the names of its own consumers carry it: its node
// and itself, each a digest, since a node's id may hold what a consumer's name may not.
type owner struct{ node, process string }

// For is a as process, one engine process of node, speaks it: a consumer it makes for itself alone
// is named after both ([API.OwnConsumer]), so that the node's next process knows what this one left
// behind ([ClearLeft]). A client of no engine process names neither, and has nothing to clear.
func (a API) For(node, process string) API {
	a.owner = owner{}
	if node != "" && process != "" {
		a.owner = owner{node: digest(node), process: digest(process)}
	}
	return a
}

// OwnConsumer names a consumer its maker alone reads ([jsprovision.MakeOwn]): what it is for, in one
// word without an underscore, whose it is ([API.For]), and the id of the one ask it was made by.
func (a API) OwnConsumer(kind, id string) string {
	if a.owner == (owner{}) {
		return kind + "_" + id
	}
	return kind + "_" + a.owner.node + "_" + a.owner.process + "_" + id
}

// OrderedConsumer is what the client calls the first consumer it makes for an ordered one whose
// NamePrefix is prefix (nats.go v1.56.0, jetstream/ordered.go getConsumerConfig): the one a maker
// that was never answered has to give up by its name.
func OrderedConsumer(prefix string) string { return prefix + "_1" }

// left reports whether another process of this client's node made the consumer called name, the
// process called spare excepted. The name is READ PART BY PART, as [API.OwnConsumer] puts it
// together, and never searched for the node: a mailbox's durable carries its topic, and one taken
// for left would be an agent's mail lost.
func (a API) left(name, spare string) bool {
	parts := strings.SplitN(name, "_", 4)
	return len(parts) == 4 && parts[1] == a.owner.node &&
		parts[2] != a.owner.process && parts[2] != digest(spare)
}

// digest is the part of a consumer's name that says a node or a process: six bytes, as a durable
// name's own (internal/queue/jetstream's consumerName).
func digest(of string) string {
	sum := sha256.Sum256([]byte(of))
	return hex.EncodeToString(sum[:6])
}

// clearAtOnce is how many streams [ClearLeft] asks about at a time: a fleet has some fifty, and
// across a link each answer is a round trip.
const clearAtOnce = 16

// ClearLeft has the broker remove the consumers other processes of js's node made for themselves
// alone, those of the process called spare excepted ("" for none), and answers how many it asked
// for. A process that ends gives up its own; one that is killed gives up none, and the broker reaps
// one only once the member holding it has stayed up for as long as it may stand idle. So a node
// that fails soon after each start would leave more at each, on a member that never reaps any
// (ADR-3656).
//
// EVERY STREAM IS ASKED ABOUT, whatever becomes of another's answer, and no removal is waited for
// ([API.DiscardNamed]): what one look misses, the node's next process or the broker's reaper finds.
func ClearLeft(ctx context.Context, js jetstream.JetStream, spare string) (int, error) {
	api, err := Of(js)
	if err != nil || api.owner == (owner{}) {
		return 0, err
	}
	meta, err := NewMeta(js)
	if err != nil {
		return 0, err
	}
	var streams []string
	if err := meta.StreamNames(ctx, func(name string) error {
		streams = append(streams, name)
		return nil
	}); err != nil {
		return 0, err
	}
	var asked atomic.Int64
	var looks errgroup.Group
	looks.SetLimit(clearAtOnce)
	for _, stream := range streams {
		looks.Go(func() error {
			var left []string
			err := meta.ConsumerNames(ctx, stream, func(name string) error {
				if api.left(name, spare) {
					left = append(left, name)
				}
				return nil
			})
			if errors.Is(err, ErrNoStream) {
				// Gone since it was listed, and its consumers with it.
				return nil
			}
			for _, name := range left {
				api.DiscardNamed(js.Conn(), stream, name)
			}
			asked.Add(int64(len(left)))
			return err
		})
	}
	failed := looks.Wait()
	return int(asked.Load()), failed
}
