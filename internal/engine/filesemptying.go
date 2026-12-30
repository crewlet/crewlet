package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// WHAT THE COMPANY'S FILES LEFT BEHIND ON THE BROKER IS TAKEN AWAY A DAY LATER, and their bucket keeps no room there from then on: each of the
// broker's servers holds it, beside the logs that are to grow. A provider's bucket is its owner's to empty. internal/objstore/move has the
// steps and what they go by, and here is the bucket that they ask.

// filesStayBehind is how long it stays there. A person who changes their mind by then has the files go back at once, since all of it is there
// still, and what is missing where they went is brought along from there.
//
// NO SETTING, since nothing of a company's would have it be another: a day is as long as it takes at most until each file was asked for once more
// where it is now ([collect.AuditInterval]), and longer than a row may take that names one of them for the first time ([objstore.RecordWithin]).
const filesStayBehind = 24 * time.Hour

// bucketBroker is what is asked of the broker about the bucket on it, declared here by its caller and satisfied by the JetStream queue.
type bucketBroker interface {
	fleetStream
	SetStreamSize(ctx context.Context, name string, bytes uint64, left bool) error
	EmptyStream(ctx context.Context, name string, through uint64, left bool) error
}

// brokersBucket is that bucket ([move.Own]), each question and write of it bounded ([filesMoveAsk]).
type brokersBucket struct {
	e      *Engine
	broker bucketBroker
	open   func(context.Context) (objstore.Backend, error)

	// ask is what the broker's servers say of what they hold of streams.
	ask func(ctx context.Context, streams []jetstream.FleetStream, copies int) (*brokerMembers, error)

	// wrote is when this node last gave it room for files, and marked since when each of its writes has met the mark of a copy that is
	// being taken anew, the last one at met, zero for none: by this machine's clock, and for whoever looks alone.
	wrote, marked, met time.Time
}

// brokersOwn is that bucket, nil on a node whose queue keeps no streams.
func (e *Engine) brokersOwn() *brokersBucket {
	broker, is := e.backends.Queue.(bucketBroker)
	if !is {
		return nil
	}
	return &brokersBucket{e: e, broker: broker, open: e.backends.brokersBucketAsItIs(e.boot), ask: e.FleetBroker().members}
}

// Name is what the fleet's record calls it.
func (*brokersBucket) Name() string { return objectsOnBroker }

// State is how the server has it that leads its stream. ONE THAT IS CLOSED FOR GOOD IS NONE: nothing can be taken out of it.
//
// WHILE IT IS USED ALL OF ITS SERVERS ARE ASKED EACH TIME whether they keep room for files in their own copies of it, and nothing is
// remembered of that: another node may have had it rest since, and given it room again that one of them refused.
func (b *brokersBucket) State(ctx context.Context, used bool) (move.OwnState, error) {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	is, there, err := bucketStream(ctx, b.broker)
	if err != nil || !there || is.Sealed {
		return move.OwnState{}, err
	}
	out := move.OwnState{Kept: true, Rests: atRest(is), First: is.First, Last: is.Last, Bytes: int64(is.Bytes)}
	if used && !out.Rests {
		servers, silent := b.ask(ctx, []jetstream.FleetStream{is}, 0)
		if silent != nil {
			return move.OwnState{}, errors.New(unheard(silent))
		}
		out.Wakes = asleep(servers, is) != ""
	}
	return out, nil
}

// Open is what is in it, to be read.
func (b *brokersBucket) Open(ctx context.Context) (objstore.Backend, error) {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	return b.open(ctx)
}

// Empty takes away what it got up to through.
func (b *brokersBucket) Empty(ctx context.Context, through uint64) error {
	return b.writes(ctx, func(ctx context.Context, left bool) error {
		return b.broker.EmptyStream(ctx, natsobj.Stream, through, left)
	})
}

// Rest has it keep no room for files. A server that may store less than its streams may take refuses even that, for its own copy or as the one
// that leads the broker's metadata for all, and has the room back once it has restarted.
func (b *brokersBucket) Rest(ctx context.Context) error {
	err := b.holds(ctx, natsobj.AtRest)
	if lacks := brokerRefuses(err); lacks != "" {
		return errors.New(lacks)
	}
	return err
}

// Wake has it take as many bytes as the whole fleet is told, or else as many as this node would make a new one with, ONCE EACH OF ITS SERVERS
// HAS THE ROOM: one that lacks it would keep its own copy as small as it is, and refuse every file from when it leads the stream. One that
// does so all the same, since it was away as that came or another stream took the room first, is given it again.
func (b *brokersBucket) Wake(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	is, _, err := bucketStream(ctx, b.broker) // One that isn't there any more has no server that keeps none.
	if err != nil {
		return err
	}
	to := int64(is.MaxBytes)
	if atRest(is) {
		if to, err = b.size(ctx); err != nil {
			return err
		}
	}
	servers, err := b.ask(ctx, []jetstream.FleetStream{is}, 0)
	if err != nil {
		return errors.New(unheard(err))
	}
	lacks := servers.tight(is, to)
	switch node := asleep(servers, is); {
	case atRest(is):
	case node == "":
		return nil // It has taken it since.
	case lacks == "" && time.Since(b.wrote) < fleetSettingsQuiet:
		return fmt.Errorf("%s hasn't given its own copy of it any yet", node)
	}
	if lacks == "" {
		err, b.wrote = b.holds(ctx, to), time.Now()
		lacks = brokerRefuses(err)
	}
	if lacks != "" {
		return fmt.Errorf("it is to take %s at most, and %s. `crewlet fleet set %s=…` has it take less", objstore.SizeAbout(to), lacks, fleetBucketSize)
	}
	return err
}

// size is how many bytes it takes at most once files are to go there again.
func (b *brokersBucket) size(ctx context.Context) (int64, error) {
	_, given, err := b.e.FleetSettings().set(ctx)
	if err != nil {
		return 0, err
	}
	over, err := given.Over(&config.Bootstrap{})
	if err != nil {
		return 0, err
	}
	if set := over.Store.Objects.NatsMaxBytes; set > 0 {
		return set, nil
	}
	return b.e.newBucketTakes(ctx), nil
}

// holds has it take so many bytes at most.
func (b *brokersBucket) holds(ctx context.Context, bytes int64) error {
	return b.writes(ctx, func(ctx context.Context, left bool) error {
		return b.broker.SetStreamSize(ctx, natsobj.Stream, uint64(bytes), left)
	})
}

// writes has write change its settings. They aren't written while a copy of it is taken anew ([jetstream.ErrCopyTakenAnew]), unless the mark of
// that has stood for so long that nobody will lift it, as the settings of the whole fleet go by it ([seenStream.left]). ONE THAT A WRITE MEETS
// AFTER NONE WAS MADE FOR A WHILE may be another's: what was to be written wasn't any more, or another node held the duty.
func (b *brokersBucket) writes(ctx context.Context, write func(ctx context.Context, left bool) error) error {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	now := time.Now()
	if now.Sub(b.met) >= filesMoveDutyTTL {
		b.marked = time.Time{}
	}
	err := write(ctx, !b.marked.IsZero() && now.Sub(b.marked) >= fleetSettingsQuiet)
	if !errors.Is(err, jetstream.ErrCopyTakenAnew) {
		b.marked = time.Time{}
		return err
	}
	if b.met = now; b.marked.IsZero() {
		b.marked = now
	}
	return err
}

// newBucketTakes is how many bytes the bucket may take that this node would make.
func (e *Engine) newBucketTakes(ctx context.Context) int64 {
	bytes, _, _ := objectsReservation(ctx, e.boot, e.backends.Queue, func(dir string) (int64, error) {
		return freeBesideWhatGivesWay(ctx, e.boot, dir)
	})
	return bytes
}

// bucketStream is the stream of the broker's bucket, as the server has it that leads it, and whether there is one.
func bucketStream(ctx context.Context, broker fleetStream) (jetstream.FleetStream, bool, error) {
	return askBriefly(ctx, func(ctx context.Context) (jetstream.FleetStream, bool, error) {
		is, err := broker.FleetStream(ctx, natsobj.Stream)
		if errors.Is(err, natsjs.ErrStreamNotFound) {
			return is, false, nil
		}
		return is, err == nil, err
	})
}

// asleep is a server that runs and keeps no room for files in its own copy of is, the bucket's stream, "" for none that says so.
func asleep(servers *brokerMembers, is jetstream.FleetStream) string {
	own := servers.own(is, nil)
	for _, server := range slices.Sorted(maps.Keys(own)) {
		if own[server].MaxBytes == natsobj.AtRest {
			return server
		}
	}
	return ""
}

// atRest reports whether s is that bucket's, which keeps no room for files as long as they are elsewhere ([natsobj.AtRest]).
func atRest(s jetstream.FleetStream) bool {
	return s.Name == natsobj.Stream && s.MaxBytes == natsobj.AtRest
}
