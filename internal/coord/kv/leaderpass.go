// How a listing reads a settled bucket: each key's newest message in ONE PASS over the
// stream leader's own copy ([jsapi.Leader.Newest]), never through a watch, whose consumer the
// broker puts on any member's copy, one that stopped being written among them (package doc,
// "A pass is read from the leader's own copy").

package kv

import (
	"context"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// passReader is a bucket whose keys a listing reads in one pass.
type passReader interface {
	// passUnder answers the newest message of the keys under any of the filters keys,
	// markers included, short of any written again before its turn ([certify]). headers
	// reads each key's headers alone. index is what the leader said before it: how far the
	// copy has to reach, and the message that shows it ([jsapi.Pass]).
	passUnder(ctx context.Context, keys []string, headers bool, index jsapi.Index) (map[string]jetstream.KeyValueEntry, error)
}

func (b settledBucket) passUnder(ctx context.Context, keys []string, headers bool, index jsapi.Index) (
	map[string]jetstream.KeyValueEntry, error) {

	leader, err := jsapi.NewLeader(b.js, bucketStream(b))
	if err != nil {
		return nil, err
	}
	pre, latest := bucketSubjects(b), map[string]jetstream.KeyValueEntry{}
	err = leader.Newest(ctx, b.passOf(keys, headers, index), func(d jsapi.Delivery) {
		key := strings.TrimPrefix(d.Subject, pre)
		latest[key] = leaderEntry{bucket: b.Bucket(), key: key, value: d.Data, revision: d.Sequence,
			created: d.Time, op: operationOfHeader(d.Header), header: d.Header}
	})
	return latest, err
}

// passOf is the pass over keys. Its consumer is waited for as one its maker alone reads is
// ([jsprovision.OwnTerm]), and its next word as long as the largest value under keys may be
// crossing: a pass of headers too, which shares its connection with other reads.
//
// A NEWEST MESSAGE THAT TAKES TIME TO CROSS A LINK IS NOT READ ALONG: up to megabytes nobody
// asked for, to spare a tenth of a second. A beat shows the end instead.
func (b settledBucket) passOf(keys []string, headers bool, index jsapi.Index) jsapi.Pass {
	mark := index.Newest
	if !headers && b.quiet(strings.TrimPrefix(mark, bucketSubjects(b))) > passIdle {
		mark = ""
	}
	filters := make([]string, len(keys))
	for i, key := range keys {
		filters[i] = bucketSubjects(b) + key
	}
	return jsapi.Pass{Filters: filters, HeadersOnly: headers, Term: b.timing.OwnTerm, UpTo: index.Last,
		Mark: mark, Quiet: b.quietUnder(keys)}
}
