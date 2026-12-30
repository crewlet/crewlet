package jetstream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// OpenRestoreMember is [OpenRestore] for a member of a cluster that is restored as a whole, whose servers a person starts one
// after the other. IT WAITS FOR NONE OF THE OTHERS, which may be minutes away: what goes over [Coordination.Conn] alone
// reaches each as soon as it is there, and [Coordination.AwaitCluster] is for once they all are.
//
// IT LEAVES NO WORD OF ITS COPIES as it stops, since it compared none ([embeddedServer.looksAfterCopies]): the engines' first start
// compares them, as after any stop that nothing is known of.
//
// ANEW is that what the store directory holds is a restore's that didn't get to its end: it goes before the server sees it, or
// a stream made under the name of one of them would begin with its files.
func OpenRestoreMember(ctx context.Context, cfg Config, anew bool) (*Coordination, error) {
	cfg.SyncAlways, cfg.restores = false, true
	if anew {
		if err := emptyStore(cfg); err != nil {
			return nil, err
		}
	}
	return startCoordination(ctx, cfg)
}

// OpenRestoreWait is this member's server on its own address WITHOUT STREAMS, for as long as the servers of a cluster wait for each
// other before a restore: what goes over [Coordination.Conn] reaches each, while none has a store open or is in a metadata group.
// One that waited with its streams would bring what an earlier restore left into the group of those that start empty.
func OpenRestoreWait(ctx context.Context, cfg Config) (*Coordination, error) {
	if cfg.ClusterPort > 0 {
		if err := routePortFree(ctx, cfg.ClusterHost, cfg.ClusterPort); err != nil {
			return nil, err
		}
	}
	waits, err := joinAsGuest(ctx, cfg, guestToWait)
	if err != nil {
		return nil, fmt.Errorf("start the broker without streams: %w", err)
	}
	c := &Coordination{owned: waits, api: jsapi.Account(), where: "this node's broker, which runs no streams"}
	if err = c.connect(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// emptyStore removes the streams in cfg's store directory, and what the last run said of them.
func emptyStore(cfg Config) error {
	lock, err := takeStore(storeOf(cfg, cfg.StoreDir, true))
	if err != nil {
		return err
	}
	defer lock.Release()
	err = errors.Join(os.RemoveAll(filepath.Join(cfg.StoreDir, server.JetStreamStoreDir)), shortcopy.Forget(cfg.StoreDir))
	if err == nil {
		err = hostbox.SyncDir(cfg.StoreDir)
	}
	if err != nil {
		return fmt.Errorf("stream.store_dir %s: remove what an unfinished restore left there: %w", cfg.StoreDir, err)
	}
	return nil
}

// AwaitCluster waits until the cluster that this member is in can serve a stream of so many copies.
func (c *Coordination) AwaitCluster(ctx context.Context, copies int) error {
	return c.owned.awaitClusterReady(ctx, c.js, copies)
}

// Group is the metadata group as this member's server knows it.
func (c *Coordination) Group() (MetaGroup, error) { return c.owned.group() }

// Died is the end of the broker that this started ([Death]), nil for an external one.
func (c *Coordination) Died() *Death {
	if c.owned == nil {
		return nil
	}
	return c.owned.death
}

// StreamsKept names the streams that the store directory dir holds files of, read without a server.
func StreamsKept(dir string) ([]string, error) {
	streams, err := streamsIn(dir)
	if err != nil {
		return nil, fmt.Errorf("stream.store_dir %s: the streams in it can't be read: %w", dir, err)
	}
	names := make([]string, 0, len(streams))
	for _, stream := range streams {
		names = append(names, filepath.Base(stream))
	}
	slices.Sort(names)
	return names, nil
}

// Stored is how many bytes the streams of the broker that this started hold on this server, which grows for as long as copies are filled.
// Zero where it can't be read.
func (c *Coordination) Stored() uint64 {
	if c == nil || c.owned == nil {
		return 0
	}
	info, err := c.owned.ns.Jsz(nil)
	if err != nil {
		return 0
	}
	return info.Store
}

// Short names each stream of the broker of which fewer than copies servers have everything, nil once none is left: only then
// may its servers stop.
//
// ITS CONSUMERS COUNT WITH IT, each of which has copies of its own: one that stops short of them loses how far its reader had got.
// THOSE THAT THE CLUSTER LISTS, which are all once a restore went on past the stream ([backup.Verified.RestoreStreams]). What a
// stream's information says of their number is no check of that: nats-server puts the number of those it lists in there.
func (c *Coordination) Short(ctx context.Context, copies int) ([]string, error) {
	meta, err := jsapi.NewMeta(c.js)
	if err != nil {
		return nil, err
	}
	var streams, short []string
	if err = meta.StreamNames(ctx, func(name string) error { streams = append(streams, name); return nil }); err != nil {
		return nil, err
	}
	for _, name := range streams {
		whole, err := c.whole(ctx, meta, name, copies)
		if err != nil {
			return nil, fmt.Errorf("jetstream: how many servers have all of %s: %w", name, err)
		}
		if !whole {
			short = append(short, name)
		}
	}
	return short, nil
}

// whole is whether copies servers have all of the stream called name.
func (c *Coordination) whole(ctx context.Context, meta *jsapi.Meta, name string, copies int) (bool, error) {
	info, err := jsapi.LookupStreamWith(ctx, c.timing, c.js, name)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return true, nil // Gone since it was listed.
	case err != nil:
		return false, err
	case !allHeld(info, nil, copies):
		return false, nil // Whatever its consumers have.
	}
	var consumers []jsapi.Consumer
	err = meta.Consumers(ctx, name, func(consumer jsapi.Consumer) error { consumers = append(consumers, consumer); return nil })
	var unread *jsapi.UnreadError
	switch {
	case errors.As(err, &unread): // One that has no leader yet.
		return false, nil
	case errors.Is(err, jsapi.ErrNoStream):
		return true, nil
	case err != nil:
		return false, err
	}
	return allHeld(info, consumers, copies), nil
}

// allHeld is whether copies servers have all of a stream, by what its leader says, and as many of each of its consumers as it has copies.
func allHeld(stream *jetstream.StreamInfo, consumers []jsapi.Consumer, copies int) bool {
	return everywhere(stream.Cluster, copies) && !slices.ContainsFunc(consumers, func(consumer jsapi.Consumer) bool {
		return consumer.Info == nil ||
			!everywhere(consumer.Info.Cluster, consumerCopies(consumer.Info.Config, stream.Config.Retention, copies))
	})
}

// consumerCopies is in how many copies nats-server keeps the consumer is, of a stream that has so many (v2.15.4, consumer.go replicas):
// ONE THAT ISN'T DURABLE IN ONE ALONE, as a reader is that an engine left behind. It is over a while after nobody reads through it.
func consumerCopies(is jetstream.ConsumerConfig, retention jetstream.RetentionPolicy, copies int) int {
	switch {
	case is.Replicas > 0:
		return min(is.Replicas, copies)
	case is.Durable == "" && retention == jetstream.LimitsPolicy:
		return 1
	}
	return copies
}

// everywhere is whether is names a leader and copies-1 others that have all that it has.
func everywhere(is *jetstream.ClusterInfo, copies int) bool {
	if is == nil || is.Leader == "" || is.Desired != nil {
		return false
	}
	has := 1
	for _, other := range is.Replicas {
		if other.Current && !other.Offline && !other.Pending && other.Lag == 0 {
			has++
		}
	}
	return has >= copies
}
