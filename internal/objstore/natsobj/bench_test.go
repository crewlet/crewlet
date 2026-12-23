package natsobj_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/objstoretest"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// BenchmarkBackend measures the broker's object store through the suite every
// backend runs, two ways.
//
// AT `stream.sync: always`, production's default, not the [js.Config] zero
// value the contract's cases use: a put's figure is the fsync per message.
// ON A MEMBER'S OWN CLIENT (`via=member`), as a data node reaches the bucket,
// and THROUGH A LEAF (`via=leaf`), as a node without `data` does: pieces
// share the one window a link is given (jsapi.LinkWindow).
// ONE MEMBER, never a cluster, which would make this package one of the solo
// half's (`go doc ./internal/solo`); natsobj/replicated measures three replicas.
func BenchmarkBackend(b *testing.B) {
	member := js.Config{SyncAlways: true}
	for _, via := range []struct {
		name   string
		client func(testing.TB, js.Config) jetstream.JetStream
		cfg    natsobj.Config
	}{
		{"member", memberClientAt, natsobj.Config{Replicas: 1}},
		{"leaf", leafClientAt, acrossLink()},
	} {
		cfg := via.cfg
		cfg.MaxBytes = benchCeiling
		b.Run("via="+via.name, func(b *testing.B) {
			objstoretest.Bench(b, func(b *testing.B) objstoretest.BenchBackend {
				return objstoretest.BenchBackend{Backend: openWith(b, via.client(b, member), cfg)}
			})
		})
	}
}

// benchCeiling is the reservation every benchmark bucket is opened with: four
// gibibytes, since the suite holds the stat case's ten thousand objects of up
// to 256 KiB at once (some 840 MiB with their metadata) and a 128 MiB object
// beside the ranged case, where the contract's cases' [testCeiling] holds a
// few pieces. A put past it is refused as the bucket filling, which a figure
// must never be made of.
const benchCeiling = 4 << 30

// BenchmarkAListing measures a listing of n names on a member's own client,
// and what it asks of the leader's subject index: the count every listing
// takes, and the names one that was not handed them all reads besides, a page a
// hundred thousand, each page a sort of them all. The names are the engine's
// own, published with their metadata alone. A million run only under
// CREWLET_BENCH_LARGE=1.
func BenchmarkAListing(b *testing.B) {
	for _, n := range []int{100_000, 1_000_000} {
		b.Run(fmt.Sprintf("names=%d", n), func(b *testing.B) {
			if n > 100_000 {
				gittest.Large(b, fmt.Sprintf("a bucket of %d objects' metadata", n))
			}
			client := memberClient(b)
			bucket := openWith(b, client, natsobj.Config{MaxBytes: benchCeiling, Replicas: 1})
			publishNames(b, client, n)
			leader, err := jsapi.NewLeader(client, natsobj.Stream)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("op=list", func(b *testing.B) {
				for b.Loop() {
					named := 0
					if err := bucket.List(b.Context(), func(objstore.Info) error { named++; return nil }); err != nil {
						b.Fatal(err)
					}
					if named != n {
						b.Fatalf("a listing named %d of %d", named, n)
					}
				}
			})
			b.Run("op=count", func(b *testing.B) {
				for b.Loop() {
					if held, _, err := leader.SubjectCount(b.Context(), natsobj.MetaSubject("")+">"); err != nil || held != n {
						b.Fatalf("the leader counted %d of %d names (%v)", held, n, err)
					}
				}
			})
			b.Run("op=names", func(b *testing.B) {
				for b.Loop() {
					if err := leader.Subjects(b.Context(), natsobj.MetaSubject("")+">",
						func(map[string]uint64) error { return nil }); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

// publishNames stores the metadata of n objects of a piece each, in windows
// acknowledged before the next, so a million fit the client's pending bound.
func publishNames(b *testing.B, client jetstream.JetStream, n int) {
	b.Helper()
	const window = 1024
	for from := 0; from < n; from += window {
		acks := make([]jetstream.PubAckFuture, 0, window)
		for range min(window, n-from) {
			name := objstore.KeyAt(time.Now()).Name()
			data, err := json.Marshal(jetstream.ObjectInfo{ObjectMeta: jetstream.ObjectMeta{Name: name,
				Opts: &jetstream.ObjectMetaOptions{ChunkSize: natsobj.MessageBytes}}, Bucket: natsobj.Bucket,
				NUID: nuid.Next(), Size: natsobj.MessageBytes, Chunks: 1,
				Digest: "SHA-256=47DEQpj8HBSa-_TImW-5JCeuQeRkm5NMpJWZG3hSuFU="})
			if err != nil {
				b.Fatal(err)
			}
			ack, err := client.PublishMsgAsync(&nats.Msg{Subject: natsobj.MetaSubject(name), Data: data,
				Header: nats.Header{jetstream.MsgRollup: {jetstream.MsgRollupSubject}}})
			if err != nil {
				b.Fatal(err)
			}
			acks = append(acks, ack)
		}
		for _, ack := range acks {
			select {
			case <-ack.Ok():
			case err := <-ack.Err():
				b.Fatal(err)
			}
		}
	}
}
