package jetstream

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
	"github.com/crewlet/crewlet/internal/words"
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
		if err := EmptyStore(cfg); err != nil {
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

// EmptyStore removes the streams in cfg's store directory, and what the last run said of them. No server may run on it.
func EmptyStore(cfg Config) error {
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

// StoreBytes is how much a broker keeps in the store directory dir: its streams, and what it kept of whole copies beside them. Nothing of what
// others have there.
func StoreBytes(dir string) (int64, error) {
	return machine.TreeBytes(filepath.Join(dir, server.JetStreamStoreDir), filepath.Join(dir, lastwhole.Dir), filepath.Join(dir, shortcopy.AsideDir))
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

// Counted is in, each with what it ends at now that the restore has written its last, and with it every other stream of the broker, which
// the restore made itself: as its leader counts it, WHICH HAS EVERY WRITE THAT WAS CONFIRMED. Asked once, as a later leader may have less.
func (c *Coordination) Counted(ctx context.Context, in []shortcopy.Restored) ([]shortcopy.Restored, error) {
	meta, err := jsapi.NewMeta(c.js)
	if err != nil {
		return nil, err
	}
	all := slices.Clone(in)
	err = meta.StreamNames(ctx, func(name string) error {
		info, unread := jsapi.LookupStreamWith(ctx, c.timing, c.js, name)
		if unread != nil {
			return fmt.Errorf("jetstream: count %s: %w", name, unread)
		}
		if i := slices.IndexFunc(all, func(r shortcopy.Restored) bool { return r.Stream == name }); i >= 0 {
			all[i].Last = info.State.LastSeq
			return nil
		}
		all = append(all, shortcopy.Restored{Stream: name, State: server.StreamState{Msgs: info.State.Msgs, FirstSeq: info.State.FirstSeq,
			FirstTime: info.State.FirstTime, LastSeq: info.State.LastSeq, LastTime: info.State.LastTime}})
		return nil
	})
	return all, err
}

// Short is each of the restored streams in that fewer than copies of the cluster's servers have, of which there are so many, nil once
// none is left: only then may they stop. By each server's own word, as it is asked, which it has as long for as ctx lasts
// ([shortcopy.ShortOfRestored]).
func (c *Coordination) Short(ctx context.Context, in []shortcopy.Restored, copies, servers int) ([]shortcopy.ShortRestored, error) {
	system, err := c.owned.auth.system.connect(c.owned.ns)
	if err != nil {
		return nil, fmt.Errorf("jetstream: connect to ask the servers what they hold: %w", err)
	}
	defer system.Close()
	return shortcopy.ShortOfRestored(ctx, system, in, copies, servers)
}

// HeldElsewhere waits until the others servers of the cluster beside this one hold every stream whole, for this one to let go of what it has
// of them ([shortcopy.HeldElsewhere]). ASKED BY ONE THAT RUNS NO STREAMS. Where nobody can say yet which streams there are, it asks again.
func (c *Coordination) HeldElsewhere(ctx context.Context, self string, others int, stood shortcopy.Stood, say func(missing string)) error {
	system, err := c.owned.auth.system.connect(c.owned.ns)
	if err != nil {
		return fmt.Errorf("jetstream: connect to ask the servers what they hold: %w", err)
	}
	defer system.Close()
	meta, err := jsapi.NewMeta(c.js)
	if err != nil {
		return err
	}
	var streams []string
	for told := false; ; {
		streams = streams[:0]
		if err = meta.StreamNames(ctx, func(name string) error { streams = append(streams, name); return nil }); err == nil {
			break
		}
		if !told {
			told = true
			say("too few of them run to say which streams there are")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(goneNamed):
		}
	}
	return shortcopy.HeldElsewhere(ctx, system, self, others, streams, stood, func(m shortcopy.Missing) { say(m.String()) })
}

// ErrStillHeld ends the wait for a stream's deletion, which not every server said that it has applied.
var ErrStillHeld = errors.New("jetstream: a server hasn't said that a deleted stream is gone there")

// goneNamed is how long [Coordination.AwaitGone] has to have asked before it names who hasn't answered: with less, one may only not have
// had the time.
const goneNamed = 2 * time.Second

// AwaitGone waits until every one of so many servers has said itself that it holds nothing of the stream, which was deleted. ONE THAT
// HEARS NOTHING MISSED THE DELETION: a stream that is made or restored under the same name meanwhile meets what that one still holds.
// It is an [ErrStillHeld] that names them where one hasn't said so within wait, or before ctx ended, whose cause it has then.
func (c *Coordination) AwaitGone(ctx context.Context, stream string, servers int, wait time.Duration) error {
	system, err := c.owned.auth.system.connect(c.owned.ns)
	if err != nil {
		return fmt.Errorf("jetstream: connect to ask the servers what they hold: %w", err)
	}
	defer system.Close()
	bound, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	began, still := time.Now(), "one of them"
	without, err := shortcopy.Without(bound, system, stream, servers)
	if time.Since(began) >= goneNamed {
		still = cmp.Or(words.And(c.besides(without)), still)
	}
	switch {
	case err != nil:
		return err
	case len(without) >= servers:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%w: %s of %s: %w", ErrStillHeld, still, stream, context.Cause(ctx))
	default:
		return fmt.Errorf("%w: %s of %s within %s", ErrStillHeld, still, stream, wait)
	}
}

// besides names the servers in the metadata group that aren't among names.
func (c *Coordination) besides(names []string) (others []string) {
	group, err := c.Group()
	if err != nil {
		return nil
	}
	for _, peer := range group.Peers {
		if peer.Name != "" && !slices.Contains(names, peer.Name) {
			others = append(others, peer.Name)
		}
	}
	return others
}
