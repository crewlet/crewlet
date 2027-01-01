package jetstream

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Coordination is a connection to the fleet's broker for a process that needs
// its coordination store and nothing else: how a `crewlet` command reaches the
// fleet's store while this node's engine is stopped. Not a queue, because a
// queue PROVISIONS its streams ([Queue.ensureStreams]), and a command has no
// business creating them on a store whose engine never booted: the first boot
// does that, under the budgets it sizes them by.
type Coordination struct {
	conn  *nats.Conn
	api   jsapi.API
	js    jetstream.JetStream
	owned *embeddedServer
	where string

	// timing and memory are what it asks a stream's room by ([Coordination.StreamBudget]).
	timing jsprovision.Timing
	memory bool
}

// OpenCoordination reaches the broker cfg describes for its coordination store
// alone: it dials an external one ([Config.URL]) or starts this node's embedded
// one, and waits for what that broker needs before a store on it can answer (a
// leaf's link, a clustered member's quorum).
//
// An embedded one is owned here ([Coordination.Close] stops it) and takes the
// store directory's lock ([StoreDirLock]), so it, the engine and another
// command refuse each other. A caller that is not the node clears the leaf
// listener in cfg, or the fleet's leaves would rejoin a broker about to go
// away. The connection is unwatched, as every [Server.Conn] one is: a command
// meets its close for good as its next request failing.
func OpenCoordination(ctx context.Context, cfg Config) (*Coordination, error) {
	if cfg.URL != "" {
		// A COMMAND'S DIAL, which is no node's data link: unmetered.
		conn, err := dial(cfg, watched{}, nil)
		if err != nil {
			return nil, fmt.Errorf("connect nats: %w", err)
		}
		js, err := cfg.API().Client(conn)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("open jetstream: %w", err)
		}
		return &Coordination{conn: conn, api: cfg.API(), js: js, timing: cfg.Clustered().Timing(),
			where: "the external broker at " + serverAddresses(cfg.URL)}, nil
	}

	c, err := startCoordination(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// THE SAME WAITS A QUEUE MAKES: a request sent before a leaf's link is
	// up, or before the metadata group has a leader, is dropped rather than
	// refused, and costs a whole ask term.
	if err := c.owned.awaitLeafReady(ctx, c.js); err != nil {
		c.Close()
		return nil, err
	}
	if err := c.owned.awaitClusterReady(ctx, c.js, cfg.Replicas); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// startCoordination starts this node's embedded broker and connects to it, waiting for nothing beyond that.
func startCoordination(ctx context.Context, cfg Config) (*Coordination, error) {
	e, err := startEmbedded(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("start embedded nats: %w", err)
	}
	c := &Coordination{owned: e, api: cfg.API(), where: "this node's broker on " + cfg.StoreDir,
		timing: cfg.Clustered().Timing(), memory: storageFor(cfg) == jetstream.MemoryStorage}
	if err := c.connect(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// OpenRestore is [OpenCoordination] for a restore into the broker: this node's
// embedded one starts with no fsync per write, and [Coordination.Seal] makes
// what it stored durable once, at the end. nats-server ends a stream restore
// whose next chunk it has not taken in five seconds, and it takes none while
// it stores the messages of the block before (server/jetstream_api.go
// processStreamRestore, v2.15.4): an fsync per message made every events
// stream of a few megabytes stall past that (crewlet/crewlet#2780). Nothing
// is acknowledged to anybody mid-restore; internal/engine's restore marker
// stands for an unsealed one. An external broker's sync is its own.
//
// CLAIM is the restore's own on the store directory, which goes to the server that starts
// there: none starts in between. Nil is that the server takes the directory itself.
func OpenRestore(ctx context.Context, cfg Config, claim *StoreClaim) (*Coordination, error) {
	cfg.SyncAlways, cfg.claimed = false, claim
	return OpenCoordination(ctx, cfg)
}

// connect opens the connection to the broker this started, and the client over it.
func (c *Coordination) connect() (err error) {
	if c.conn, err = c.owned.connect(watched{}, c.owned.auth.engine); err != nil {
		return fmt.Errorf("connect nats: %w", err)
	}
	if c.js, err = c.api.Client(c.conn); err != nil {
		return fmt.Errorf("open jetstream: %w", err)
	}
	return nil
}

// JetStream is the client the coordination store is built over ([Coordination.API]).
func (c *Coordination) JetStream() jetstream.JetStream { return c.js }

// Conn is the connection the client rides, and API the JetStream API it
// addresses, for a caller speaking the server's protocol past the client: a
// restore's stream snapshots (internal/backup).
func (c *Coordination) Conn() *nats.Conn { return c.conn }

// External reports whether this dialled a broker somebody else runs rather
// than starting this node's own.
func (c *Coordination) External() bool { return c.owned == nil }

// OneServer reports whether the broker says that it is a server in no cluster, which keeps one copy of a stream: one that is in a cluster names
// that to whoever connects. A server alone that was given such a name does too, which [Coordination.KeepsCopies] finds out. False without a
// connection, over which nobody says anything.
func (c *Coordination) OneServer() bool {
	return c.conn.IsConnected() && c.conn.ConnectedClusterName() == ""
}

// API is the JetStream API this addresses the broker's by.
func (c *Coordination) API() jsapi.API { return c.api }

// Where names the broker this reached: the external broker's addresses (never
// stream.url itself, which may carry a password) or this node's store
// directory.
func (c *Coordination) Where() string { return c.where }

// ErrStillStopping is a broker of this process that hasn't stopped in the time that it had.
var ErrStillStopping = errors.New("jetstream: the embedded broker hasn't stopped")

// Seal is [Coordination.CloseWithin] that makes everything the broker this started
// wrote durable before it returns: every file and directory of its store
// directory is synced once the server has stopped, while its lock is still
// held. An external broker is only closed: its durability is its own.
func (c *Coordination) Seal(within time.Duration) error {
	if err := c.stop(within, func(dir string) error { return syncTree(dir, syncPath) }); err != nil {
		return fmt.Errorf("jetstream: make the broker's store durable: %w", err)
	}
	return nil
}

// CloseWithin is [Coordination.Close] for a process that ends then, and gives the broker only so long to stop: [ErrStillStopping] after that. IT STOPS ON
// and keeps its store's lock, which both end with the process. nats-server v2.15.4 can take a quarter of an hour once its groups are stuck.
func (c *Coordination) CloseWithin(within time.Duration) error { return c.stop(within, nil) }

// stop closes c and gives its broker so long to stop. What sync takes after that has no bound: it is the disk's, and gets on.
func (c *Coordination) stop(within time.Duration, sync func(dir string) error) error {
	if c == nil {
		return nil
	}
	owned := c.owned
	c.owned = nil
	c.Close()
	if owned == nil {
		return nil
	}
	down, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- owned.shutdownSynced(func(dir string) error {
			close(down)
			if sync == nil {
				return nil
			}
			return sync(dir)
		})
	}()
	select {
	case <-down:
	case err := <-ended: // One without a directory of its own has nothing to sync.
		return err
	case <-time.After(within):
		return fmt.Errorf("%w after %s", ErrStillStopping, within)
	}
	return <-ended
}

// syncTree hands sync every regular file under dir, then every directory,
// deepest first, so each file's bytes and each entry naming it are on the
// disk. A file gone before it is synced is one the server's late write
// replaced ([Server.Shutdown]): its directory's sync covers the rename.
func syncTree(dir string, sync func(path string) error) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist) && path != dir:
			return nil
		case err != nil:
			return err
		case d.IsDir():
			dirs = append(dirs, path)
			return nil
		case d.Type().IsRegular():
			return sync(path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) {
		if err := sync(d); err != nil {
			return err
		}
	}
	return nil
}

// syncPath syncs the file or directory at path, if it is still there.
func syncPath(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}

// Close closes the connection and stops the broker this started, if it
// started one. Safe on nil and safe twice.
func (c *Coordination) Close() {
	if c == nil {
		return
	}
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	if c.owned != nil {
		c.owned.shutdown()
		c.owned = nil
	}
}
