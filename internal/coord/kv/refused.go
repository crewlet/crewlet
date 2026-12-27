package kv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// getThoughRefused is [getLatest] of a key that has to be read while a member refuses every
// read of a leader: one whose list of streams stopped does until it restarts, whoever asks, and
// where it leads the bucket nobody else answers. A refusal has the leader name the value another
// way ([namedByLeader]), and both are asked again until ctx ends, or for the client's own bound.
//
// NOT EVERY READ'S WAY. With it a node that can't make a consumer or a stream would go on
// reading its leases, and so keep its seats; what is read so says why at its call.
func getThoughRefused(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	key string) (jetstream.KeyValueEntry, error) {

	b, ok := kv.(settledBucket)
	if !ok {
		return nil, fmt.Errorf("coord/kv: read %s/%s: not a bucket settled where it was opened", kv.Bucket(), key)
	}
	read, err := newLeaderReader(js, kv)
	if err != nil {
		return nil, err
	}
	read.leader = read.leader.Heeding()
	if _, set := ctx.Deadline(); !set {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, js.Options().DefaultTimeout)
		defer cancel()
	}
	return jsprovision.ThroughElection(ctx, bucketStream(kv), func(ctx context.Context) (jetstream.KeyValueEntry, error) {
		kve, err := read.live(ctx, key)
		if !errors.Is(err, jsapi.ErrRefused) {
			return kve, err
		}
		if kve, err = namedByLeader(ctx, b, key); err == nil || errors.Is(err, errTaken) {
			return kve, err
		}
		// Asked again as in an election, which it may be: the refusal says no more than that.
		return nil, fmt.Errorf("%w; and by its leader's word: %w", jsapi.ClientError(server.NewJSClusterNotAvailError()), err)
	})
}

// nowhere is a revision that no key is at, the highest the server reads from a write.
const nowhere = math.MaxInt64

// errTaken is a write at [nowhere] that was not refused. It is never tried again, and what it
// wrote holds no value, so whoever reads the key next is told that it can't be read.
var errTaken = errors.New("coord/kv: a write at a revision that no key is at was taken")

// namedByLeader is key's live value by its leader's word, asked for with no request that a member
// can refuse in the leader's place: the leader refuses a write at [nowhere] and names the key's
// newest revision, and any replica answers the message under that number. None holds another
// message there, so one that is behind can only fail to find it.
//
// WHATEVER ISN'T A VALUE IS AN ERROR, never [jetstream.ErrKeyNotFound]. A leader also names 0 for
// a message its store can't read, and would take a write at 0 over it (nats-server v2.15.4,
// TestACreateThroughALeaderThatCannotReadTheKeyReplacesNothing).
func namedByLeader(ctx context.Context, b settledBucket, key string) (jetstream.KeyValueEntry, error) {
	subject, err := putSubject(b, key)
	if err != nil {
		return nil, err
	}
	arrival := jsapi.Arrival(b.holding.of(key).sized()+kvHeaderBytes, b.pace)
	ctx, cancel := context.WithTimeout(ctx, jsprovision.ReadTerm+arrival)
	defer cancel()
	ack, err := b.js.PublishMsg(ctx, &nats.Msg{Subject: subject}, jetstream.WithExpectLastSequencePerSubject(nowhere))
	if err == nil {
		return nil, fmt.Errorf("%w: %s in %s, as revision %d", errTaken, key, b.Bucket(), ack.Sequence)
	}
	revision, named := newestNamed(err)
	if !named {
		return nil, fmt.Errorf("coord/kv: ask the leader of %s for the newest revision of %s: %w", b.Bucket(), key, err)
	}
	if revision == 0 {
		return nil, fmt.Errorf("coord/kv: the leader of %s has no value of %s, or can't read it", b.Bucket(), key)
	}
	kve, err := b.GetRevision(ctx, key, revision)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil, fmt.Errorf("coord/kv: %s: whoever was asked for revision %d of %s has none there", b.Bucket(), revision, key)
	}
	if err != nil {
		return nil, fmt.Errorf("coord/kv: read revision %d of %s in %s: %w", revision, key, b.Bucket(), err)
	}
	return kve, nil
}

// newestNamed is the revision a leader's refusal of a write at another one names, false for any
// other error: while an earlier write of the key is in flight, the refusal names none.
func newestNamed(err error) (uint64, bool) {
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		return 0, false
	}
	_, said, _ := strings.Cut(refusal.Description, ": ")
	revision, err := strconv.ParseUint(said, 10, 64)
	return revision, err == nil
}
